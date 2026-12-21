package agentmailbox

import (
	"context"
	"fmt"
)

var _ DirectTerminalStore = (*MemoryStore)(nil)

func (s *MemoryStore) ReadDirectTerminal(ctx context.Context, key DirectExecutionKey) (Message, bool, error) {
	if err := contextErr(ctx); err != nil {
		return Message{}, false, err
	}
	key, err := key.normalize()
	if err != nil {
		return Message{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	message, ok := s.directTerminals[key]
	if !ok {
		if session := s.sessions[key.ParentSessionID]; session != nil {
			var winner Message
			for _, candidate := range session.messages {
				if err := selectDirectTerminal(key, &winner, candidate); err != nil {
					return Message{}, false, err
				}
			}
			message, ok = winner, winner.MessageID != ""
		}
	}
	return message, ok, nil
}

func (s *MemoryStore) CommitDirectTerminal(ctx context.Context, candidate Message) (Message, bool, error) {
	if err := contextErr(ctx); err != nil {
		return Message{}, false, err
	}
	candidate, key, err := normalizeDirectTerminal(candidate)
	if err != nil {
		return Message{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, purged := s.purgedSessions[key.ParentSessionID]; purged {
		return Message{}, false, fmt.Errorf("%w: parent session %s is already purged", ErrPurgeBlocked, key.ParentSessionID)
	}
	if winner, found := s.directTerminals[key]; found {
		return winner, false, nil
	}
	var winner Message
	if session := s.sessions[key.ParentSessionID]; session != nil {
		for _, message := range session.messages {
			if err := selectDirectTerminal(key, &winner, message); err != nil {
				return Message{}, false, err
			}
		}
	}
	inserted := winner.MessageID == ""
	if inserted {
		winner, _, err = s.appendLocked(candidate)
		if err != nil {
			return Message{}, false, err
		}
	}
	if s.directTerminals == nil {
		s.directTerminals = make(map[DirectExecutionKey]Message)
	}
	s.directTerminals[key] = winner
	return winner, inserted, nil
}
