package agentmailbox

import (
	"context"
	"fmt"
	"strings"
)

// MemoryStore implements the close-intent protocol for host/unit tests. It is
// deliberately not a durability guarantee; production close receipts require
// SQLiteStore (or another durable implementation).
var _ DurableDirectCloseStore = (*MemoryStore)(nil)

func (s *MemoryStore) BeginDirectClose(ctx context.Context, key DirectExecutionKey, reason string) (DirectCloseIntent, error) {
	if err := contextErr(ctx); err != nil {
		return DirectCloseIntent{}, err
	}
	key, err := key.normalize()
	if err != nil {
		return DirectCloseIntent{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: close reason is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requiredKey := key.ParentSessionID + "\x00" + key.OriginTurnID
	if _, ok := s.required[requiredKey][key.TaskID]; !ok {
		return DirectCloseIntent{}, fmt.Errorf("agentmailbox: required direct task is not accepted")
	}
	if _, ok := s.directBindings[directBindingMapKey(key)]; !ok {
		for _, other := range s.directBindings {
			if other.ParentSessionID == key.ParentSessionID &&
				other.OriginTurnID == key.OriginTurnID &&
				other.TaskID == key.TaskID {
				return DirectCloseIntent{}, ErrDirectExecutionMismatch
			}
		}
	}
	if s.directCloses == nil {
		s.directCloses = make(map[DirectExecutionKey]DirectCloseIntent)
	}
	if existing, ok := s.directCloses[key]; ok {
		return existing, nil
	}
	intent := DirectCloseIntent{
		Key:       key,
		RequestID: "close-" + key.messageID(),
		Reason:    reason,
		Phase:     DirectClosePhaseRequested,
	}
	s.directCloses[key] = intent
	return intent, nil
}

func (s *MemoryStore) HasDirectClose(ctx context.Context, key DirectExecutionKey) (bool, error) {
	if err := contextErr(ctx); err != nil {
		return false, err
	}
	key, err := key.normalize()
	if err != nil {
		return false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	intent, ok := s.directCloses[key]
	return ok && intent.Phase != DirectClosePhaseClosed, nil
}

func (s *MemoryStore) CompleteDirectClose(ctx context.Context, key DirectExecutionKey) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	key, err := key.normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	intent, ok := s.directCloses[key]
	if !ok {
		return fmt.Errorf("agentmailbox: close intent is missing")
	}
	if _, ok := s.directTerminals[key]; !ok {
		return fmt.Errorf("agentmailbox: close has no durable terminal")
	}
	intent.Phase = DirectClosePhaseClosed
	s.directCloses[key] = intent
	return nil
}
