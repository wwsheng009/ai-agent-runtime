package supervision

// WakeReasonWaitFeedback remains the historical reason string carried by
// persisted wake rows. New progress deliveries are plain partial reports; the
// constant is kept so old rows and resume prompts still classify correctly.
const WakeReasonWaitFeedback = "wait_feedback"
