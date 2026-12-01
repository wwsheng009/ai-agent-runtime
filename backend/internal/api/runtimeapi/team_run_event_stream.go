package runtimeapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func (h *Handler) StreamTeamRunEvents(w http.ResponseWriter, r *http.Request) {
	identity, ok := h.requireTeamProductIdentity(w, r)
	if !ok {
		return
	}
	run, err := h.teamProductStoreRun(r, identity, mux.Vars(r)["id"])
	if err != nil {
		writeTeamProductStoreError(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeTeamProductError(w, r, http.StatusInternalServerError, "TEAM_RUN_EVENT_STREAM_UNSUPPORTED",
			"streaming is unsupported by this response writer", "unavailable", false)
		return
	}
	afterSeq := int64(0)
	rawCursor := strings.TrimSpace(firstNonEmptyString(r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after_seq"), r.URL.Query().Get("after")))
	if rawCursor != "" {
		afterSeq, err = strconv.ParseInt(rawCursor, 10, 64)
		if err != nil || afterSeq < 0 {
			writeTeamProductError(w, r, http.StatusBadRequest, "TEAM_PRODUCT_INVALID", "invalid event cursor", "validation", false)
			return
		}
	}
	store := h.getTeamStore()
	if store == nil {
		writeTeamProductError(w, r, http.StatusServiceUnavailable, "TEAM_PRODUCT_RESOURCES_UNAVAILABLE",
			"Team store is unavailable", "unavailable", true)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		events := []team.TeamEventRecord{}
		if strings.TrimSpace(run.LegacyTeamID) != "" {
			events, err = store.ListTeamEvents(r.Context(), team.TeamEventFilter{
				TeamID: run.LegacyTeamID, AfterSeq: afterSeq, Limit: 100,
			})
			if err != nil {
				return
			}
		}
		for _, event := range events {
			payload, marshalErr := json.Marshal(event)
			if marshalErr != nil {
				continue
			}
			afterSeq = event.Seq
			if _, writeErr := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.Seq, event.Type, payload); writeErr != nil {
				return
			}
		}
		if len(events) > 0 {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		case <-heartbeat.C:
			if _, writeErr := fmt.Fprint(w, ": keepalive\n\n"); writeErr != nil {
				return
			}
			flusher.Flush()
		}
	}
}
