package runtimehost

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestTeamSummarySessionIsolatedAndPurgedOnCancellation(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			var storage chat.SessionStorage = chat.NewInMemoryStorage()
			if backend == "sqlite" {
				db, err := chat.NewSQLiteSessionStorage(chat.DefaultPersistentSessionStorageConfig(t.TempDir()))
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.CloseStorage()) })
				storage = db
			}
			manager := chat.NewSessionManager(storage, nil)
			t.Cleanup(manager.Stop)
			hub := chat.NewSessionHub(nil)
			t.Cleanup(hub.StopAll)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			lead, err := manager.Create(ctx, "actual-lead")
			require.NoError(t, err)
			allowed := map[string]string{
				sessionmeta.WorkspacePath: t.TempDir(), "team_run_workspace_id": "workspace-a",
				sessionmeta.UsageTenantID: "tenant", sessionmeta.UsageProjectID: "project",
				sessionmeta.ProviderName: "provider", sessionmeta.Model: "model", sessionmeta.ReasoningEffort: "high",
			}
			for key, value := range allowed {
				lead.SetContext(key, value)
			}
			excluded := []string{sessionmeta.ActiveTeamID, sessionmeta.ActiveTeamTaskID, sessionmeta.PermissionMode,
				sessionmeta.SystemPromptFrozen, "unrelated"}
			for _, key := range excluded {
				lead.SetContext(key, "not-for-summary")
			}
			lead.AddMessage(types.Message{Role: "user", Content: "private lead history"})
			require.NoError(t, manager.Update(ctx, lead))
			var temporaryID string
			_, err = WithTeamSummarySession(ctx, manager, hub, lead.ID, func(id string, route *chat.RunRouteOverride) (*team.SessionResult, error) {
				temporaryID = id
				require.NotEqual(t, lead.ID, id)
				temporary, err := manager.Get(ctx, id)
				require.NoError(t, err)
				require.Equal(t, lead.UserID, temporary.UserID)
				require.Empty(t, temporary.History)
				for key, value := range allowed {
					require.Equal(t, value, temporary.Metadata.Context[key], key)
				}
				for _, key := range excluded {
					require.NotContains(t, temporary.Metadata.Context, key)
				}
				require.Equal(t, true, temporary.Metadata.Context[sessionmeta.DisableTools])
				require.Equal(t, &chat.RunRouteOverride{
					Provider: "provider", Model: "model", ReasoningEffort: "high", DisableTools: true, DisableSkillRoute: true,
				}, route)
				cancel()
				return nil, ctx.Err()
			})
			require.ErrorIs(t, err, context.Canceled)
			require.NotEmpty(t, temporaryID)
			_, err = manager.Get(context.Background(), temporaryID)
			require.Error(t, err)
			sessions, err := manager.List(context.Background(), lead.UserID)
			require.NoError(t, err)
			require.Len(t, sessions, 1)
			require.Equal(t, lead.ID, sessions[0].ID)
		})
	}
}

func TestTeamSummarySessionRequiresExistingLead(t *testing.T) {
	manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(manager.Stop)
	hub := chat.NewSessionHub(nil)
	t.Cleanup(hub.StopAll)
	_, err := WithTeamSummarySession(context.Background(), manager, hub, "missing", func(string, *chat.RunRouteOverride) (*team.SessionResult, error) {
		t.Fatal("summary must not be submitted without a real lead")
		return nil, nil
	})
	require.ErrorContains(t, err, "load summary lead")
}
