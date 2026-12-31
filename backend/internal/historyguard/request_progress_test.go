package historyguard

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestProgressMergeCompletesSameRequest(t *testing.T) {
	base := RequestProgress{SessionID: "same"}
	legacy := RequestCount{Provider: "p", Model: "m", Count: 1, Sent: SentWindow{Known: true, Users: 1}}
	full := legacy
	full.Sent.Codex = CodexInput{Items: 1, Users: 1}
	source := legacy
	source.UserRequests = 1
	complete := full
	complete.UserRequests = 1
	for _, test := range []struct {
		name              string
		left, right, want RequestCount
	}{
		{"no source", legacy, full, full},
		{"separate source", source, full, complete},
		{"no snapshot", RequestCount{Provider: "p", Model: "m", Count: 1}, full, full},
		{"later request", complete, legacy.Next(RequestFromAssistant), legacy.Next(RequestFromAssistant)},
	} {
		t.Run(test.name, func(t *testing.T) {
			left, right := base.With(test.left), base.With(test.right)
			for _, merged := range []RequestProgress{left.Merge(right), right.Merge(left)} {
				require.Equal(t, test.want, merged.Get("p", "m"))
				require.Equal(t, merged, merged.Merge(left).Merge(right))
			}
			require.Equal(t, test.left, left.Get("p", "m"))
			require.Equal(t, test.right, right.Get("p", "m"))
		})
	}
	reset := base.NextWindow().Record("p", "m")
	require.Equal(t, reset, reset.Merge(base.With(complete)))
	require.Equal(t, reset, base.With(complete).Merge(reset))
}
