package runtimeapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
)

func TestAnalyticsSessionMonitorHistoryScopedArchive(t *testing.T) {
	ctx := context.Background()
	store := chat.NewInMemoryStorage()
	h := newRuntimeLogTestHandler()
	manager := chat.NewSessionManager(store, nil)
	defer manager.Stop()
	h.SetSessionManager(manager)
	h.SetUsageAnalyticsDBPath(filepath.Join(t.TempDir(), "usage.sqlite"))
	t.Cleanup(detachUsageAnalyticsService)
	scope := UsageScope{TenantID: "org", ProjectID: "proj", WorkspaceID: "space", UserID: "owner"}
	h.SetScopeResolverConfig(ScopeResolverConfig{Enabled: true, APIKeyScopes: map[string]UsageScope{
		"owner": scope, "other": {TenantID: "other"},
	}})
	s := chat.NewSession(scope.UserID)
	require.NoError(t, store.Save(ctx, s))
	h.stampSessionUsageScope(ctx, s, scope)
	r := mux.NewRouter()
	h.RegisterRoutes(r)
	b := historyguard.BudgetRequest{Thread: "private-thread", Provider: "p", Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(5)}}
	a, err := b.Reserve(chat.WithBudgetOwner(ctx, store, s.ID), historyguard.Send{Bytes: 220})
	require.NoError(t, err)
	require.NoError(t, a.Finish(ctx, historyguard.Outcome{Success: true}))
	h.getRuntimeEventBus().Publish(events.Event{Type: usageanalytics.EventSessionEnd, SessionID: s.ID})
	detachUsageAnalyticsService()
	get := func(key, extra string, code int) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/runtime/analytics/sessions/"+s.ID+"/monitor-history?provider=p&generation=1"+extra, nil)
		req.Header.Set("X-API-Key", key)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, code, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "private-thread")
		return rec.Body.String()
	}
	var page usageanalytics.MonitorHistory
	require.NoError(t, json.Unmarshal([]byte(get("owner", "&window_id=0", 200)), &page))
	require.NotEmpty(t, page.ArchiveID)
	require.Len(t, page.Requests, 1)
	require.Equal(t, 220, page.Requests[0].Bytes)
	get("owner", "&limit=51", 400)
	get("owner", "&archive_id=stale", 404)
	get("owner", "&workspace_id=other", 404)
	get("other", "&tenant_id=org&archive_id="+page.ArchiveID, 404)
	h.SetAdminAuthRequired(true)
	get("owner", "", 403)
}

func TestAnalyticsSessionMonitorScope(t *testing.T) {
	ctx := context.Background()
	store := chat.NewInMemoryStorage()
	h := &Handler{sessionManager: chat.NewSessionManager(store, nil)}
	defer h.sessionManager.Stop()
	scope := UsageScope{TenantID: "t", ProjectID: "p", UserID: "u", WorkspaceID: "w"}
	h.SetScopeResolverConfig(ScopeResolverConfig{Enabled: true, APIKeyScopes: map[string]UsageScope{"fixture": scope}})
	create := func(owner UsageScope) string {
		s := chat.NewSession(owner.UserID)
		require.NoError(t, store.Save(ctx, s))
		h.stampSessionUsageScope(ctx, s, owner)
		b := historyguard.BudgetRequest{Thread: s.ID, Provider: "p", Policy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(95)}}
		_, err := b.Reserve(chat.WithBudgetOwner(ctx, store, s.ID), historyguard.Send{})
		require.NoError(t, err)
		return s.ID
	}
	id := create(scope)
	for _, tc := range []struct {
		key, query string
		allowed    bool
	}{
		{"fixture", "", true}, {"fixture", "?tenant_id=t", true}, {"fixture", "?workspace_id=w", true}, {"fixture", "?user_id=other", false},
	} {
		req := httptest.NewRequest("GET", "/"+tc.query, nil)
		req.Header.Set("X-API-Key", tc.key)
		rows := []usageanalytics.SessionRollup{{SessionID: "analytics", RuntimeSessionID: id}}
		var detail usageanalytics.SessionUsageDetail
		h.attachSessionMonitors(req, rows, &detail)
		require.Equal(t, tc.allowed, rows[0].Budget != nil, tc.query)
		require.Equal(t, tc.allowed, detail.SessionMetrics != nil, tc.query)
	}
	for _, key := range []string{"tenant_id", "project_id", "workspace_id", "user_id", "unbound"} {
		other := scope
		switch key {
		case "tenant_id":
			other.TenantID = "other"
		case "project_id":
			other.ProjectID = "other"
		case "workspace_id":
			other.WorkspaceID = "other"
		case "user_id":
			other.UserID = "other"
		default:
			other = UsageScope{UserID: "u"}
		}
		req := httptest.NewRequest("GET", "/?"+key+"=other", nil)
		req.Header.Set("X-API-Key", "fixture")
		rows := []usageanalytics.SessionRollup{{SessionID: create(other)}}
		var detail usageanalytics.SessionUsageDetail
		h.attachSessionMonitors(req, rows, &detail)
		require.Nil(t, rows[0].Budget, key)
		require.Nil(t, detail.SessionMetrics, key)
	}
}
