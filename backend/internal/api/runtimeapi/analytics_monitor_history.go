package runtimeapi

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func parseMonitorQuery(v url.Values) (usageanalytics.MonitorQuery, bool) {
	q := usageanalytics.MonitorQuery{Provider: strings.TrimSpace(v.Get("provider"))}
	var err error
	q.Generation, err = strconv.Atoi(v.Get("generation"))
	if q.Provider == "" || err != nil || q.Generation < 1 {
		return q, false
	}
	if v.Has("before") {
		q.Before, err = strconv.ParseInt(v.Get("before"), 10, 64)
		if err != nil || q.Before <= 0 {
			return q, false
		}
	}
	if v.Has("limit") {
		q.Limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil || q.Limit <= 0 || q.Limit > 50 {
			return q, false
		}
	}
	if v.Has("window_id") {
		window, err := strconv.Atoi(v.Get("window_id"))
		if err != nil || window < 0 {
			return q, false
		}
		q.WindowID = &window
	}
	return q, true
}

// GetAnalyticsMonitorHistory rechecks the local owner and live ledger on every
// page. A client-supplied archive ID can reject a stale page, never select one.
func (h *Handler) GetAnalyticsMonitorHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if err := h.authorizeUsageAdmin(r); err != nil {
		h.writeError(w, http.StatusForbidden, err)
		return
	}
	id := chat.NormalizeSessionID(mux.Vars(r)["id"])
	v := r.URL.Query()
	q, ok := parseMonitorQuery(v)
	if id == "" || !ok {
		h.writeError(w, http.StatusBadRequest, errors.New(errors.ErrValidationFailed, "invalid monitor query"))
		return
	}
	var detail usageanalytics.SessionUsageDetail
	if err := h.attachSessionMonitors(r, []usageanalytics.SessionRollup{{SessionID: id}}, &detail); err != nil {
		h.writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	missing := errors.New(errors.ErrAPINotFound, "session monitor unavailable")
	m := detail.SessionMetrics
	if m == nil || v.Has("archive_id") && v.Get("archive_id") != m.ArchiveID {
		h.writeError(w, http.StatusNotFound, missing)
		return
	}
	service := h.ensureUsageAnalyticsService(w)
	if service == nil {
		return
	}
	ctx, cancel := sessionStoreQueryContext(r)
	defer cancel()
	out, err := service.MonitorHistory(ctx, id, m, q)
	if usageanalytics.IsNotFound(err) {
		h.writeError(w, http.StatusNotFound, missing)
		return
	}
	if err != nil {
		h.writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeJSON(w, http.StatusOK, out)
}
