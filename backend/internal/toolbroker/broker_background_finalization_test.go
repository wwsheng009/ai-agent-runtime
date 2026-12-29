package toolbroker

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func requiredJobTestContext() context.Context {
	ctx := context.Background()
	ctx = toolctx.WithSessionID(ctx, "session-required-job")
	ctx = toolctx.WithTurnID(ctx, "turn-required-job")
	ctx = toolctx.WithEpisodeID(ctx, "episode-required-job")
	return ctx
}

func TestBrokerJobStartRequiredPolicyCapturesParentIdentity(t *testing.T) {
	manager := background.NewManager(background.Config{
		StorePath: filepath.Join(t.TempDir(), "background.sqlite"),
		LogDir:    filepath.Join(t.TempDir(), "logs"),
	})
	t.Cleanup(func() { _ = manager.Close() })
	broker := &Broker{Background: manager}

	ctx := requiredJobTestContext()
	raw, metadata, err := broker.Execute(ctx, "session-required-job", ToolJobStart, map[string]interface{}{
		"command":             "echo required",
		"finalization_policy": "required",
	})
	require.NoError(t, err)

	result, ok := raw.(BackgroundTaskResult)
	require.True(t, ok)
	require.Equal(t, background.JobPolicyRequired, result.FinalizationPolicy)
	require.Equal(t, "turn-required-job", result.ParentTurnID)
	require.Equal(t, "episode-required-job", result.ParentEpisodeID)
	require.Equal(t, string(background.JobPolicyRequired), metadata["finalization_policy"])
	require.Equal(t, "turn-required-job", metadata["parent_turn_id"])
	require.Equal(t, "episode-required-job", metadata["parent_episode_id"])

	job, err := manager.GetJob(ctx, result.JobID)
	require.NoError(t, err)
	origin := background.JobOriginFromMetadata(job.Metadata)
	require.Equal(t, string(background.JobPolicyRequired), origin.FinalizationPolicy)
	require.Equal(t, "turn-required-job", origin.ParentTurnID)
	require.Equal(t, "episode-required-job", origin.ParentEpisodeID)
	requireFinishedTestJob(t, broker, result.JobID)
}

func TestBrokerJobStartDefaultPolicyStaysDetached(t *testing.T) {
	manager := background.NewManager(background.Config{LogDir: filepath.Join(t.TempDir(), "logs")})
	t.Cleanup(func() { _ = manager.Close() })
	broker := &Broker{Background: manager}

	raw, metadata, err := broker.Execute(context.Background(), "session-detached-job", ToolJobStart, map[string]interface{}{
		"command": "echo detached",
	})
	require.NoError(t, err)
	result, ok := raw.(BackgroundTaskResult)
	require.True(t, ok)
	require.Equal(t, background.JobPolicyDetached, result.FinalizationPolicy)
	require.Equal(t, string(background.JobPolicyDetached), metadata["finalization_policy"])
	requireFinishedTestJob(t, broker, result.JobID)
}

func TestBrokerJobStartMailboxDefaultsAndOverrides(t *testing.T) {
	manager := background.NewManager(background.Config{StorePath: filepath.Join(t.TempDir(), "jobs.sqlite")})
	t.Cleanup(func() { _ = manager.Close() })
	broker := &Broker{Background: manager}
	ctx := toolctx.WithJobMailbox(requiredJobTestContext(), "session-required-job", "turn-required-job", "episode-required-job")
	var jobs []string
	for _, test := range []struct {
		ctx    context.Context
		policy string
		want   background.JobFinalizationPolicy
	}{
		{ctx, "", background.JobPolicyRequired},
		{ctx, "detached", background.JobPolicyDetached},
		{ctx, "explicit_followup", background.JobPolicyExplicitFollowup},
		{toolctx.WithTurnID(ctx, "another-turn"), "", background.JobPolicyDetached},
		{requiredJobTestContext(), "", background.JobPolicyDetached},
	} {
		args := map[string]interface{}{"command": "echo mailbox"}
		if test.policy != "" {
			args["finalization_policy"] = test.policy
		}
		raw, metadata, err := broker.Execute(test.ctx, "session-required-job", ToolJobStart, args)
		require.NoError(t, err)
		result := raw.(BackgroundTaskResult)
		jobs = append(jobs, result.JobID)
		require.Equal(t, test.want, result.FinalizationPolicy)
		require.Equal(t, string(test.want), metadata["finalization_policy"])
	}
	// Detached runners can still own Windows log handles after manager.Close.
	for _, id := range jobs {
		requireFinishedTestJob(t, broker, id)
	}
}

func TestBrokerJobStartRequiredFailsClosedWithoutResumeIdentity(t *testing.T) {
	manager := background.NewManager(background.Config{
		StorePath: filepath.Join(t.TempDir(), "background.sqlite"),
		LogDir:    filepath.Join(t.TempDir(), "logs"),
	})
	t.Cleanup(func() { _ = manager.Close() })
	broker := &Broker{Background: manager}

	_, _, err := broker.Execute(context.Background(), "session-no-identity", ToolJobStart, map[string]interface{}{
		"command":             "echo no-identity",
		"finalization_policy": "required",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "turn and episode identity")
}

func TestBrokerJobStartRejectsUnknownFinalizationPolicy(t *testing.T) {
	manager := background.NewManager(background.Config{LogDir: filepath.Join(t.TempDir(), "logs")})
	t.Cleanup(func() { _ = manager.Close() })
	broker := &Broker{Background: manager}

	_, _, err := broker.Execute(context.Background(), "session-invalid-policy", ToolJobStart, map[string]interface{}{
		"command":             "echo invalid",
		"finalization_policy": "sometimes",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported finalization_policy")
}
