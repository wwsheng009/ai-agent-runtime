package commands

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	config "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

func TestChatCapabilitiesRecoverAfterExclusiveMailboxLock(t *testing.T) {
	if testing.Short() {
		t.Skip("holds an exclusive SQLite lock for the full mailbox startup timeout")
	}
	home := isolateInitHome(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(home)
	isolateProcessMCPManager(t)
	configPath := filepath.Join(home, "runtime.json")
	require.NoError(t, os.WriteFile(configPath, []byte("{}"), 0o600))
	cfg := &config.Config{
		SkillsRuntime: &config.SkillsRuntimeConfig{ConfigFile: configPath},
		AICLI: &config.AICLIConfig{
			MCP: &config.AICLIMCPConfig{ConfigFile: filepath.Join(home, "absent-mcp.yaml")},
		},
	}
	manager, userID, dir, err := newChatSessionManager(t.TempDir())
	require.NoError(t, err)
	defer manager.Stop()
	opts := &chatCommandOptions{NoInteractive: true, OutputFormat: "json", SessionFeaturesRequested: true}
	session, finish, err := bootstrapChatSessionShell(cfg, opts, nil, &chatPersistenceState{
		runtimeSessionManager: manager,
		sessionUserID:         userID,
		resolvedSessionDir:    dir,
	}, &chatRuntimeState{
		providerName:    "codex_ee",
		provider:        config.Provider{Enabled: true, Protocol: "codex", BaseURL: "https://example.com"},
		adapter:         &adapter.CodexAdapter{},
		modelName:       "gpt-5.2-code",
		reasoningEffort: "medium",
		baseURL:         "https://example.com/v1/responses",
		retryCfg:        defaultRetryConfig(),
		requestTimeout:  15 * time.Second,
	})
	require.NoError(t, err)
	sessionID := session.RuntimeSession.ID
	require.NotEmpty(t, sessionID)

	path := resolveLocalChatAgentMailboxStorePath(session, nil)
	require.Equal(t, filepath.Join(dir, "runtime", "agent_mailbox", "default.sqlite"), path)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	lock, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	_, err = lock.Exec("BEGIN EXCLUSIVE")
	require.NoError(t, err)

	start, cleanup := prepareChatCapabilitiesAsync(cfg, opts, session, finish)
	defer cleanup()
	start()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	err = awaitChatCapabilities(ctx, session)
	require.ErrorIs(t, err, errLocalChatMailboxInit)
	require.True(t, transientChatMailboxInitError(err))
	require.Nil(t, session.LocalRuntimeHost)
	require.Nil(t, session.ChatToolManager)
	require.NotEmpty(t, session.capabilityInitError())

	// Resolve the executor without submitting (or replaying) a chat message.
	_, err = lock.Exec("ROLLBACK")
	require.NoError(t, err)
	exec, err := ensureChatExecutor(session)
	require.NoError(t, err)
	require.IsType(t, &aicliActorChatExecutor{}, exec)
	require.Equal(t, sessionID, session.RuntimeSession.ID)
	require.Empty(t, session.capabilityInitError())
	require.NotNil(t, session.ChatToolManager)
	require.NotNil(t, session.LocalRuntimeHost)
	mailbox := session.LocalRuntimeHost.AgentMailbox
	require.IsType(t, &agentmailbox.SQLiteStore{}, mailbox)
	_, err = mailbox.ReadAfter(ctx, sessionID, agentmailbox.ConsumerParent, 0, 1)
	require.NoError(t, err)

	// The host's cleanup must replace the one for unmounted tools.
	cleanup()
	_, err = mailbox.ReadAfter(context.Background(), sessionID, agentmailbox.ConsumerParent, 0, 1)
	require.ErrorContains(t, err, "closed")
}
