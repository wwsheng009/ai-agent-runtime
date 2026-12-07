package commands

import "context"

// maybeScheduleWaitFeedback is retained only for callers that still route the
// turn-end hook; progress is owned by partial reports and the 5-minute sweep.
func (h *localChatRuntimeHost) maybeScheduleWaitFeedback(context.Context, string) {}
