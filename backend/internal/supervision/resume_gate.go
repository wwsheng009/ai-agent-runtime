package supervision

// ResumeGate* is the vocabulary for the resume_gate rejection reason.
const (
	ResumeGateConcurrency  = "concurrency"
	ResumeGateDepth        = "depth"
	ResumeGateVisibility   = "visibility"
	ResumeGateQueueDepth   = "queue_depth"
	ResumeGateQueueTimeout = "queue_timeout"
)
