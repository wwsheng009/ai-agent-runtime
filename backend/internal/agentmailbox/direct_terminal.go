package agentmailbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrDirectTerminalMissing   = fmt.Errorf("agentmailbox: required direct execution has no durable terminal")
	ErrDirectExecutionMismatch = fmt.Errorf("agentmailbox: direct execution binding does not match")
	ErrRequiredTaskConflict    = fmt.Errorf("agentmailbox: direct required task is already registered")
)

// DirectExecutionKey deliberately excludes the result. ExecutionGeneration is
// the fencing dimension that prevents a late run from writing into a later
// execution of the same task binding. Existing records default to generation
// one.
type DirectExecutionKey struct {
	ParentSessionID     string
	OriginTurnID        string
	TaskID              string
	ExecutionGeneration int64
}

func (k DirectExecutionKey) normalize() (DirectExecutionKey, error) {
	parent, turn, task, err := normalizeRequiredTaskValues(k.ParentSessionID, k.OriginTurnID, k.TaskID)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	if k.ExecutionGeneration <= 0 {
		k.ExecutionGeneration = 1
	}
	return DirectExecutionKey{
		ParentSessionID:     parent,
		OriginTurnID:        turn,
		TaskID:              task,
		ExecutionGeneration: k.ExecutionGeneration,
	}, nil
}

func (k DirectExecutionKey) messageID() string {
	// StableMessageID's result fields are constants here, never the candidate's
	// status, trace or timestamp. All candidates for K contend for one slot.
	// Keep generation one byte-for-byte compatible with the first implementation
	// while making later generations distinct.
	generation := k.ExecutionGeneration
	if generation <= 0 {
		generation = 1
	}
	resultVersion := "direct-v1\x00" + k.OriginTurnID
	if generation != 1 {
		resultVersion += fmt.Sprintf("\x00generation=%d", generation)
	}
	return StableMessageID(k.TaskID, k.ParentSessionID, generation, KindTerminal, "", resultVersion)
}

// DirectTerminalStore arbitrates live/replay candidates for a direct child.
// A durable implementation commits the immutable winner and its outbox in the
// same transaction. MemoryStore implements the contract only for local tests;
// it is not evidence of persistence for a close receipt.
type DirectTerminalStore interface {
	CommitDirectTerminal(context.Context, Message) (Message, bool, error)
	ReadDirectTerminal(context.Context, DirectExecutionKey) (Message, bool, error)
}

// DirectExecutionBindingStore persists the immutable execution generation
// assigned when a direct child becomes a required task. Hosts use it to carry
// the same fencing key through completion, close and recovery.
type DirectExecutionBindingStore interface {
	RegisterDirectRequiredTask(context.Context, DirectExecutionKey) (DirectExecutionKey, error)
	ResolveDirectRequiredTask(context.Context, DirectExecutionKey) (DirectExecutionKey, bool, error)
	ListDirectRequiredExecutions(context.Context, string, string) ([]DirectExecutionKey, error)
	UnregisterDirectRequiredTask(context.Context, DirectExecutionKey) error
}

// resolveDirectExecutionKey recovers the durable fencing generation when a
// restored child has not yet re-persisted its session context. A single
// matching binding is safe to adopt. Multiple generations are deliberately
// ambiguous: choosing the latest one could route a late completion into the
// wrong execution, so callers must fail closed.
func resolveDirectExecutionKey(ctx context.Context, store Store, requested DirectExecutionKey) (DirectExecutionKey, error) {
	parent, turn, task, err := normalizeRequiredTaskValues(
		requested.ParentSessionID, requested.OriginTurnID, requested.TaskID,
	)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	normalized := DirectExecutionKey{
		ParentSessionID:     parent,
		OriginTurnID:        turn,
		TaskID:              task,
		ExecutionGeneration: requested.ExecutionGeneration,
	}
	resolver, ok := store.(DirectExecutionBindingStore)
	if !ok || resolver == nil {
		if normalized.ExecutionGeneration <= 0 {
			normalized.ExecutionGeneration = 1
		}
		return normalized, nil
	}
	executions, err := resolver.ListDirectRequiredExecutions(ctx, parent, turn)
	if err != nil {
		return DirectExecutionKey{}, err
	}
	matches := make([]DirectExecutionKey, 0, len(executions))
	for _, execution := range executions {
		if execution.TaskID == task {
			matches = append(matches, execution)
		}
	}
	if normalized.ExecutionGeneration > 0 {
		for _, execution := range matches {
			if execution.ExecutionGeneration == normalized.ExecutionGeneration {
				return execution, nil
			}
		}
		if len(matches) > 0 {
			return DirectExecutionKey{}, ErrDirectExecutionMismatch
		}
		return normalized, nil
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return DirectExecutionKey{}, ErrDirectExecutionMismatch
	}
	normalized.ExecutionGeneration = 1
	return normalized, nil
}

// VerifyRequiredDirectTerminal checks only this exact required execution. It
// never infers cancellation from actor/session lifecycle state. A legacy
// terminal is adopted through the same transaction before success is returned.
func VerifyRequiredDirectTerminal(ctx context.Context, store Store, key DirectExecutionKey) (Message, bool, error) {
	key, err := resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return Message{}, false, err
	}
	requiredStore, ok := store.(RequiredTaskStore)
	if !ok || requiredStore == nil {
		return Message{}, false, fmt.Errorf("agentmailbox: required-task store is not configured")
	}
	required, err := requiredStore.ListRequiredTasks(ctx, key.ParentSessionID, key.OriginTurnID)
	if err != nil {
		return Message{}, false, err
	}
	foundRequired := false
	for _, taskID := range required {
		if strings.TrimSpace(taskID) == key.TaskID {
			foundRequired = true
			break
		}
	}
	if !foundRequired {
		return Message{}, false, nil
	}
	if resolver, ok := store.(DirectExecutionBindingStore); ok && resolver != nil {
		bound, found, resolveErr := resolver.ResolveDirectRequiredTask(ctx, key)
		if resolveErr != nil {
			return Message{}, false, resolveErr
		}
		if !found {
			return Message{}, true, ErrDirectExecutionMismatch
		}
		if found && bound.ExecutionGeneration != key.ExecutionGeneration {
			return Message{}, false, ErrDirectExecutionMismatch
		}
	}
	terminalStore, ok := store.(DirectTerminalStore)
	if !ok || terminalStore == nil {
		return Message{}, true, fmt.Errorf("agentmailbox: direct terminal arbitration is not supported")
	}
	message, found, err := terminalStore.ReadDirectTerminal(ctx, key)
	if err != nil {
		return Message{}, true, err
	}
	if !found {
		return Message{}, true, ErrDirectTerminalMissing
	}
	winner, _, err := terminalStore.CommitDirectTerminal(ctx, message)
	return winner, true, err
}

// CommitDirectTerminal preserves the transport compatibility of unbound legacy
// reports, but never treats those reports as a versioned execution receipt.
func CommitDirectTerminal(ctx context.Context, store Store, msg Message) error {
	if store == nil {
		return fmt.Errorf("agentmailbox: direct terminal store is not configured")
	}
	if strings.TrimSpace(msg.OriginTurnID) == "" {
		return EnqueueOrAppend(ctx, store, msg)
	}
	key, err := resolveDirectExecutionKey(ctx, store, DirectExecutionKey{
		ParentSessionID:     msg.ParentSessionID,
		OriginTurnID:        msg.OriginTurnID,
		TaskID:              msg.TaskID,
		ExecutionGeneration: msg.ExecutionGeneration,
	})
	if err != nil {
		return err
	}
	msg.ExecutionGeneration = key.ExecutionGeneration
	committer, ok := store.(DirectTerminalStore)
	if !ok {
		return fmt.Errorf("agentmailbox: direct terminal arbitration is not supported")
	}
	_, _, err = committer.CommitDirectTerminal(ctx, msg)
	return err
}

// NewDirectCanceledTerminal constructs the only terminal candidate that a
// close coordinator may synthesize. Callers must provide independent evidence
// that the close was accepted and the old owner has finished; this constructor
// deliberately does not inspect runtime/session lifecycle state.
func NewDirectCanceledTerminal(key DirectExecutionKey, reason string) (Message, error) {
	key, err := key.normalize()
	if err != nil {
		return Message{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "agent_session_closed"
	}
	message, _, err := normalizeDirectTerminal(Message{
		MessageID:           key.messageID(),
		ParentSessionID:     key.ParentSessionID,
		OriginTurnID:        key.OriginTurnID,
		ExecutionGeneration: key.ExecutionGeneration,
		TaskID:              key.TaskID,
		ChildID:             key.TaskID,
		Kind:                KindTerminal,
		Status:              StatusCanceled,
		Summary:             fmt.Sprintf("Subagent %s canceled (%s)", key.TaskID, reason),
		ErrorClass:          "canceled",
		CreatedAt:           time.Now().UTC(),
	})
	return message, err
}

// CommitDirectCancellation commits a close fallback through the same
// arbitration path as natural completion. It must only be called after the
// host has proved that cancellation took effect and no live finalizer remains.
func CommitDirectCancellation(ctx context.Context, store Store, key DirectExecutionKey, reason string) (Message, bool, error) {
	candidate, err := NewDirectCanceledTerminal(key, reason)
	if err != nil {
		return Message{}, false, err
	}
	committer, ok := store.(DirectTerminalStore)
	if !ok || committer == nil {
		return Message{}, false, fmt.Errorf("agentmailbox: direct terminal arbitration is not supported")
	}
	return committer.CommitDirectTerminal(ctx, candidate)
}

// ReconcileDirectClose verifies the exact required execution and, only when
// cancellationEvidence is true, commits the explicit canceled fallback. It
// never infers cancellation from a missing actor, stopped session, or read
// timeout. A caller can complete the durable close intent after this returns
// successfully.
func ReconcileDirectClose(ctx context.Context, store Store, key DirectExecutionKey, cancellationEvidence bool, reason string) (Message, bool, error) {
	var err error
	key, err = resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return Message{}, false, err
	}
	message, required, err := VerifyRequiredDirectTerminal(ctx, store, key)
	if !required || err == nil {
		return message, required, err
	}
	if !errors.Is(err, ErrDirectTerminalMissing) || !cancellationEvidence {
		return message, required, err
	}
	if _, _, commitErr := CommitDirectCancellation(ctx, store, key, reason); commitErr != nil {
		// A SQLite commit response can be ambiguous. Re-read the exact K before
		// surfacing failure so a committed winner is not mistaken for loss.
		if winner, stillRequired, verifyErr := VerifyRequiredDirectTerminal(ctx, store, key); verifyErr == nil {
			return winner, stillRequired, nil
		} else {
			return Message{}, stillRequired, errors.Join(commitErr, verifyErr)
		}
	}
	return VerifyRequiredDirectTerminal(ctx, store, key)
}

// CompleteRequiredDirectClose marks the intent complete after its terminal
// has been verified. The helper intentionally does not silently accept a
// non-durable store.
func CompleteRequiredDirectClose(ctx context.Context, store Store, key DirectExecutionKey) error {
	durable, ok := store.(DurableDirectCloseStore)
	if !ok || durable == nil {
		return fmt.Errorf("agentmailbox: durable direct close store is unavailable")
	}
	resolved, err := resolveDirectExecutionKey(ctx, store, key)
	if err != nil {
		return err
	}
	return durable.CompleteDirectClose(ctx, resolved)
}

func normalizeDirectTerminal(msg Message) (Message, DirectExecutionKey, error) {
	key, err := (DirectExecutionKey{
		ParentSessionID:     msg.ParentSessionID,
		OriginTurnID:        msg.OriginTurnID,
		TaskID:              msg.TaskID,
		ExecutionGeneration: msg.ExecutionGeneration,
	}).normalize()
	if err != nil {
		return Message{}, key, err
	}
	msg.ParentSessionID, msg.OriginTurnID, msg.TaskID = key.ParentSessionID, key.OriginTurnID, key.TaskID
	msg.ExecutionGeneration = key.ExecutionGeneration
	if msg.Kind != KindTerminal || (strings.TrimSpace(msg.ChildID) != "" && strings.TrimSpace(msg.ChildID) != key.TaskID) {
		return Message{}, key, fmt.Errorf("agentmailbox: direct terminal requires a matching child task")
	}
	msg.ChildID = key.TaskID
	msg.MessageID, msg.Seq = key.messageID(), 0
	msg, err = msg.Normalize()
	return msg, key, err
}

// selectDirectTerminal adopts a uniquely attributable old message/outbox using
// its ORIGINAL id and snapshot. Empty turn identities or conflicting historical
// results are unknown, not permission to emit a second result.
func selectDirectTerminal(key DirectExecutionKey, winner *Message, candidate Message) error {
	if candidate.ParentSessionID != key.ParentSessionID ||
		candidate.Kind != KindTerminal || candidate.TaskID != key.TaskID {
		return nil
	}
	if candidate.OriginTurnID == "" {
		return fmt.Errorf("%w: direct task has an unbound legacy terminal", ErrMessageConflict)
	}
	if candidate.OriginTurnID != key.OriginTurnID {
		return nil
	}
	candidateGeneration := effectiveExecutionGeneration(candidate)
	if candidateGeneration != key.ExecutionGeneration {
		return nil
	}
	if candidate.ExecutionGeneration == 0 {
		candidate.ExecutionGeneration = key.ExecutionGeneration
	}
	if winner.MessageID != "" && !SameMessagePayload(*winner, candidate) {
		return fmt.Errorf("%w: direct execution has conflicting terminals", ErrMessageConflict)
	}
	*winner = candidate
	return nil
}

func decodeDirectTerminal(payload string) (Message, error) {
	message, err := unmarshalStoredMessage([]byte(payload))
	if err != nil {
		return Message{}, fmt.Errorf("agentmailbox: decode direct terminal: %w", err)
	}
	return message.Normalize()
}
