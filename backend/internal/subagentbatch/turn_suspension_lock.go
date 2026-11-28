package subagentbatch

import (
	"strings"
	"sync"
)

// turnSuspensionMutationLocks serializes the read-modify-write merge of one
// parked-turn record inside this process. It does not replace the session
// lease: cross-process safety still depends on only one session owner writing.
// The lock closes the common same-process races between concurrent dispatches,
// host-side child parking and run-end settlement.
type turnSuspensionMutationLock struct {
	mu   sync.Mutex
	refs int
}

var turnSuspensionMutationRegistry = struct {
	sync.Mutex
	locks map[string]*turnSuspensionMutationLock
}{
	locks: map[string]*turnSuspensionMutationLock{},
}

// LockTurnSuspensionMutation returns an unlock function for one
// (session, turn) read-modify-write section. Empty identities are a no-op.
func LockTurnSuspensionMutation(sessionID, turnID string) func() {
	sessionID = strings.TrimSpace(sessionID)
	turnID = strings.TrimSpace(turnID)
	if sessionID == "" || turnID == "" {
		return func() {}
	}
	key := sessionID + "\x00" + turnID

	turnSuspensionMutationRegistry.Lock()
	entry := turnSuspensionMutationRegistry.locks[key]
	if entry == nil {
		entry = &turnSuspensionMutationLock{}
		turnSuspensionMutationRegistry.locks[key] = entry
	}
	entry.refs++
	turnSuspensionMutationRegistry.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		turnSuspensionMutationRegistry.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(turnSuspensionMutationRegistry.locks, key)
		}
		turnSuspensionMutationRegistry.Unlock()
	}
}
