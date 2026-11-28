package subagentbatch

import (
	"testing"
	"time"
)

func TestLockTurnSuspensionMutationSerializesSameRecord(t *testing.T) {
	unlock := LockTurnSuspensionMutation("sess-lock", "turn-lock")
	acquired := make(chan struct{})
	go func() {
		unlockNext := LockTurnSuspensionMutation("sess-lock", "turn-lock")
		close(acquired)
		unlockNext()
	}()

	select {
	case <-acquired:
		t.Fatal("a second mutation lock must wait for the first holder")
	case <-time.After(30 * time.Millisecond):
	}

	unlock()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("mutation lock was not released")
	}
}

func TestLockTurnSuspensionMutationDifferentTurnsDoNotBlock(t *testing.T) {
	unlockA := LockTurnSuspensionMutation("sess-lock", "turn-a")
	defer unlockA()

	acquired := make(chan struct{})
	go func() {
		unlockB := LockTurnSuspensionMutation("sess-lock", "turn-b")
		close(acquired)
		unlockB()
	}()

	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("different turn identities must not share the mutation lock")
	}
}
