package runtimeapi

import ()

// TestAPIResumeAdmissionProjectsLateSuspensionOntoStaleRuntimeState pins the
// dispatch-before-park repair end to end: the runtime state cache may still say
// finalized/idle after the parent run ended, while the durable suspension lands
// later. Admission must read the ledger as the source of truth and deliver the
// settled wake instead of retrying forever.
// TestRuntimeParkedProjectionUsesDurableSuspension pins the UI read path: the
// banner/state projection must not depend on the stale RuntimeState cache.
// TestAPIRunnableFallsBackToDurableParkedSnapshot pins the admission gate: the
// actor in-memory summary is not allowed to keep a durable parked turn
// unrunnable. Even with no live actor (evicted/restart), the ledger-backed
// snapshot must authorize the dispatcher attempt.
// TestParkedStateRepairWorkerConvergesRuntimeCache pins the write side of the
// cache/ledger convergence: the durable suspension is projected into the actor
// RuntimeState by the lifecycle-owned repair worker, not by a request/event
// stack.
