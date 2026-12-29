package agentcoord

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestShellWaitNoticeSurvivesReplayAndDoesNotConsumeLateResult(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mail.sqlite")
	box, err := agentmailbox.OpenSQLiteStore(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = box.Close() })
	until := time.Now().UTC()
	now := until.Add(-time.Nanosecond)
	parent := NewParentCoordinator(box)
	parent.Now = func() time.Time { return now }
	parent.RequiredJobs = func(context.Context, string, string) ([]RequiredJob, error) {
		return []RequiredJob{{ID: "job", WaitUntil: until}}, nil
	}
	check := func() Decision {
		d, err := parent.TurnDecision(ctx, "parent", "turn-1")
		require.NoError(t, err)
		return d
	}
	generic, _, err := box.Append(ctx, mailboxMessage("generic", "job", agentmailbox.KindProgress, agentmailbox.StatusRunning))
	require.NoError(t, err)
	require.NoError(t, parent.Ack(ctx, "parent", generic.Seq))
	before := check()
	require.Equal(t, "background_job_pending", before.Reason)
	require.False(t, before.HasShellWaitNotices())
	require.Zero(t, before.WakeSeq)

	now = until
	due := check()
	require.True(t, due.HasShellWaitNotices())
	require.False(t, due.Finalize)
	require.Zero(t, due.WakeSeq)
	text, _, err := parent.UnreadPrompt(ctx, "parent")
	require.NoError(t, err)
	require.Empty(t, text, "deciding alone must not publish")
	require.NoError(t, due.PublishShellWaitNotices(ctx, box))
	require.NoError(t, box.Close())
	box, err = agentmailbox.OpenSQLiteStore(path)
	require.NoError(t, err)
	parent.Mailbox = box
	require.NoError(t, due.PublishShellWaitNotices(ctx, box))
	unread := check()
	require.False(t, unread.HasShellWaitNotices())
	require.False(t, unread.Finalize)
	require.Equal(t, generic.Seq+1, unread.WakeSeq)
	page, err := parent.ReadNew(ctx, "parent", generic.Seq, 10)
	require.NoError(t, err)
	require.Len(t, page.Progress, 1)
	require.Empty(t, page.Messages)
	require.NoError(t, parent.Ack(ctx, "parent", page.Progress[0].Seq))
	require.True(t, check().Finalize)

	// A real completion at the end of the resumed run supersedes the notice.
	done, _, err := box.Append(ctx, mailboxMessage("result", "job", agentmailbox.KindTerminal, agentmailbox.StatusFailed))
	require.NoError(t, err)
	late := check()
	require.False(t, late.Finalize)
	require.Equal(t, "unconsumed_results", late.Reason)
	require.Equal(t, []string{"job"}, late.MissingResults)
	require.Empty(t, late.PendingJobs)
	require.Equal(t, done.Seq, late.WakeSeq)
	require.NoError(t, parent.Ack(ctx, "parent", done.Seq))
	require.True(t, check().Finalize)
}

func TestShellWaitBudgetNeverReleasesChildrenOrExplicitJobs(t *testing.T) {
	ctx := t.Context()
	box := agentmailbox.NewMemoryStore()
	parent := NewParentCoordinator(box)
	until := time.Now().UTC().Add(-time.Hour)
	parent.RequiredJobs = func(context.Context, string, string) ([]RequiredJob, error) {
		return []RequiredJob{
			{ID: "slow", WaitUntil: until},
			{ID: "explicit", StartedAt: until},
			{ID: "finished", WaitUntil: until},
		}, nil
	}
	parent.Required = func(context.Context, string, string) ([]string, error) {
		return []string{"child"}, nil
	}
	check := func() Decision {
		d, err := parent.TurnDecision(ctx, "parent", "turn-1")
		require.NoError(t, err)
		return d
	}
	appendMessage(t, box, mailboxMessage("early", "finished", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	d := check()
	require.Equal(t, "pending_tasks", d.Reason)
	require.Len(t, d.PendingJobs, 2)
	require.Equal(t, []string{"finished"}, d.MissingResults)
	require.NoError(t, d.PublishShellWaitNotices(ctx, box))
	page, err := parent.ReadNew(ctx, "parent", 0, 10)
	require.NoError(t, err)
	require.Len(t, page.Progress, 1)
	require.Equal(t, "slow", page.Progress[0].TaskID)
	require.NoError(t, parent.Ack(ctx, "parent", page.Progress[0].Seq))
	d = check()
	require.False(t, d.Finalize)
	require.ElementsMatch(t, []string{"child", "explicit"}, d.Pending)
	require.False(t, d.HasShellWaitNotices())
	require.Zero(t, d.WakeSeq)
	done := appendMessage(t, box, mailboxMessage("explicit-done", "explicit", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	require.NoError(t, parent.Ack(ctx, "parent", done.Seq))
	require.Equal(t, "pending_children", check().Reason)
	child := appendMessage(t, box, mailboxMessage("child-done", "child", agentmailbox.KindTerminal, agentmailbox.StatusCompleted))
	require.False(t, check().Finalize)
	require.NoError(t, parent.Ack(ctx, "parent", child.Seq))
	require.True(t, check().Finalize)
}
