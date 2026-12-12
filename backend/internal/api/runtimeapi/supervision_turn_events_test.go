package runtimeapi

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestPublishTurnResumedPersistsStartPhase pins the API host's wake-start edge:
// the event must be appended to the session event store with a seq, not only
// published on the live bus, and it must be distinguishable from the later
// settled closure by phase.
func TestPublishTurnResumedPersistsStartPhase(t *testing.T) {
	store := chat.NewInMemoryRuntimeStore(8)
	handler := &Handler{sessionEventStore: store}
	var live []runtimeevents.Event
	handler.getRuntimeEventBus().Subscribe(runtimeevents.EventTurnResumed, func(event runtimeevents.Event) {
		live = append(live, event)
	})

	handler.publishTurnResumed(supervision.ResumeAnnouncement{
		TurnID:          "turn-api-resume",
		ParentSessionID: "session-api-resume",
		RootScopeID:     "session-api-resume",
		Trigger:         supervision.ResumeTriggerTerminal,
		WakeReasons:     []string{supervision.WakeReasonObligationSettled},
		WakeIDs:         []string{"wake-api-resume"},
		PendingCount:    0,
		Status:          "completed",
		Terminal:        true,
		Summary:         "settled",
	})

	require.Len(t, live, 1)
	require.Equal(t, "started", live[0].Payload["phase"])
	require.NotZero(t, live[0].Payload["seq"])

	persisted, err := store.ListEvents(context.Background(), "session-api-resume", 0, 0)
	require.NoError(t, err)
	require.Len(t, persisted, 1)
	require.Equal(t, runtimeevents.EventTurnResumed, persisted[0].Type)
	require.Equal(t, "started", persisted[0].Payload["phase"])
	require.NotZero(t, persisted[0].Payload["seq"])
}

func TestAPITurnResumeAnnouncesOnlyAcceptedDelivery(t *testing.T) {
	markerErr := supervision.NewAcceptedDeliveryError(errors.New("marker unavailable"), true)
	for _, tc := range []struct {
		name      string
		attention string
		partial   bool
		err       error
		wantEvent bool
	}{
		{"terminal", "", false, nil, true},
		{"attention", supervision.TurnAttentionUnknown, false, nil, true},
		{"accepted marker error", supervision.TurnAttentionUnknown, false, markerErr, true},
		{"rejected", supervision.TurnAttentionUnknown, false, errors.New("not accepted"), false},
		{"partial", "", true, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := chat.NewInMemoryRuntimeStore(8)
			handler := &Handler{sessionEventStore: store}
			var live []runtimeevents.Event
			handler.getRuntimeEventBus().Subscribe(runtimeevents.EventTurnResumed, func(e runtimeevents.Event) { live = append(live, e) })
			handler.supervisionWake = &supervision.ResumeDispatcher{
				DeliverResume: func(_ context.Context, session, root string, _ *supervision.Digest, _ []string, rc *supervision.ResumeContext) error {
					require.Equal(t, "parent", session)
					require.Equal(t, "parent", root)
					require.Equal(t, tc.attention, rc.Attention)
					return tc.err
				},
			}
			err := handler.injectTurnResume(ctx, supervision.ResumeDelivery{
				Record:    &subagentbatch.TurnSuspension{SessionID: "parent", TurnID: "turn", EpisodeID: "episode"},
				Views:     []subagentbatch.ObligationView{{ID: "child", State: subagentbatch.ObligationSucceeded, Terminal: true}},
				Verdict:   subagentbatch.TurnJoinVerdict{Total: 1, Known: 1, Terminal: 1},
				Attention: tc.attention, Partial: tc.partial,
			})
			if tc.err == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.err)
			}
			persisted, err := store.ListEvents(ctx, "parent", 0, 0)
			require.NoError(t, err)
			if !tc.wantEvent {
				require.Empty(t, live)
				require.Empty(t, persisted)
				return
			}
			require.Len(t, live, 1)
			require.Len(t, persisted, 1)
			payload := persisted[0].Payload
			require.Equal(t, "started", payload["phase"])
			require.NotZero(t, payload["seq"])
			if tc.attention != "" {
				require.Equal(t, supervision.ResumeTriggerAttention, payload["trigger"])
				require.Equal(t, "needs_attention", payload["status"])
				require.Equal(t, false, payload["terminal"])
			} else {
				require.Equal(t, supervision.ResumeTriggerTerminal, payload["trigger"])
				require.Equal(t, true, payload["terminal"])
			}
		})
	}
}
