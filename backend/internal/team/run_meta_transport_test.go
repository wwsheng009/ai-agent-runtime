package team

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWantsStreamingTransport(t *testing.T) {
	require.False(t, WantsStreamingTransport(nil))
	require.False(t, WantsStreamingTransport(&RunMeta{Source: "agent_chat"}))
	require.False(t, WantsStreamingTransport(&RunMeta{Team: &TeamRunMeta{TeamID: "teamrun_1"}}))
	require.True(t, WantsStreamingTransport(&RunMeta{Team: &TeamRunMeta{
		TeamID: "teamrun_1", CurrentTaskID: "task_1",
	}}))
	require.True(t, WantsStreamingTransport(NewFinalSummaryRunMeta()))
}
