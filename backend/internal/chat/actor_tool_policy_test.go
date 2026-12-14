package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
)

func TestSessionActorToolExecutionPolicyUsesLiveAgentPolicy(t *testing.T) {
	store := NewInMemoryStorage()
	session := NewSession("policy-test-user")
	require.NoError(t, store.Save(context.Background(), session))

	policy := runtimepolicy.NewToolExecutionPolicy(nil, false)
	apiAgent := agent.NewAgent(&agent.Config{Name: "policy-test", Model: "test-model"}, nil)
	apiAgent.SetToolExecutionPolicy(policy)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: store,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	require.Same(t, policy, actor.ToolExecutionPolicy(),
		"host preflight must reuse the exact policy the live agent enforces")
	require.Nil(t, (*SessionActor)(nil).ToolExecutionPolicy())
}
