package agentcoord

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

func TestRequiredJobRecoveryUsesActualUnreadIDs(t *testing.T) {
	first := agentmailbox.Message{TaskID: "job_1", ResultBody: "private stdout"}
	second := agentmailbox.Message{TaskID: "job_2", Summary: "private command"}
	d := Decision{jobReports: []agentmailbox.Message{first, second}}
	states := map[string]JobView{"job_1": {}, "job_2": {Offset: 12}}
	view := func(m agentmailbox.Message) JobView { return states[m.TaskID] }
	var recovery JobOutputRecovery
	body, err := d.RequiredOutputPrompt(view, &recovery, true)
	require.NoError(t, err)
	require.Contains(t, body, "job_id=job_1 offset=0")
	require.Contains(t, body, "job_id=job_2 offset=12")
	require.NotContains(t, body, "private")

	// Consuming one job is progress even at the same offset on the other.
	states["job_1"] = JobView{Delivered: true}
	body, err = d.RequiredOutputPrompt(view, &recovery, true)
	require.NoError(t, err)
	require.NotContains(t, body, "job_id=job_1")
	require.Contains(t, body, "job_id=job_2 offset=12")

	d.jobReports = []agentmailbox.Message{second, first}
	states["job_2"] = JobView{Handle: "job_ref_changed", Offset: 12}
	_, err = d.RequiredOutputPrompt(view, &recovery, true)
	require.ErrorContains(t, err, "no read progress; job_id=job_2 offset=12")
	require.NotContains(t, err.Error(), "private")
}
