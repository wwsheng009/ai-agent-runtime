package commands

import (
	"testing"

	"github.com/stretchr/testify/require"

	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/sessionmeta"
)

func TestFrozenSystemPromptContractVersionInvalidatesLegacyHead(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	runtimeSession.SetContext(sessionmeta.SystemPromptFrozen, "old supervision-ledger prompt")
	runtimeSession.SetContext(sessionmeta.SystemPromptContractVersion, "supervision-v1")

	session := &ChatSession{RuntimeSession: runtimeSession}
	require.Empty(t, loadFrozenChatSystemPrompt(runtimeSession, session),
		"an old frozen head must not survive the mailbox-v2 contract change")
	_, ok := runtimeSession.GetContext(sessionmeta.SystemPromptFrozen)
	require.False(t, ok)
	_, ok = runtimeSession.GetContext(sessionmeta.SystemPromptContractVersion)
	require.False(t, ok)
}

func TestFrozenSystemPromptContractVersionAnchorsCurrentHead(t *testing.T) {
	runtimeSession := runtimechat.NewSession("tester")
	session := &ChatSession{RuntimeSession: runtimeSession}
	storeFrozenChatSystemPrompt(runtimeSession, session, "mailbox-v2 head")

	require.Equal(t, "mailbox-v2 head", loadFrozenChatSystemPrompt(runtimeSession, session))
	require.Equal(t, sessionmeta.CurrentSystemPromptContractVersion,
		sessionmeta.String(runtimeSession.Metadata.Context, sessionmeta.SystemPromptContractVersion))
}
