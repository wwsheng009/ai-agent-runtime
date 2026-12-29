package contextmgr

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/factledger"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// CompactionLedgerIntent contains only the frozen writes, not the transcript
// or any native replay blocks. It is independent of project memory refresh.
type CompactionLedgerIntent struct {
	OperationID string
	SessionID   string
	Destination string
	Checkpoint  *artifact.Checkpoint
	Facts       []factledger.Fact

	// Bound by a durable session store only after COMMIT. Delivery must use
	// the committed row, including on the synchronous path.
	Dispatch func(context.Context, *Manager) error `json:"-"`
}

func (m *Manager) CompactionDestination() string {
	if m != nil {
		if store, ok := m.Ledger.(interface{ CompactionDestination() string }); ok {
			return store.CompactionDestination()
		}
	}
	return ""
}

func (m *Manager) PrepareCompactionLedger(operationID, sessionID, taskID string, segment []types.Message, checkpoint *artifact.Checkpoint) *CompactionLedgerIntent {
	sessionID = strings.TrimSpace(sessionID)
	if m == nil || sessionID == "" || m.factLedger() == nil {
		return nil
	}
	facts := compactionFacts("", sessionID, taskID, segment)
	if checkpoint == nil && len(facts) == 0 {
		return nil
	}
	if checkpoint != nil {
		checkpoint.CreatedAt = time.Now().UTC()
	}
	return &CompactionLedgerIntent{
		OperationID: operationID, SessionID: sessionID, Destination: m.CompactionDestination(),
		Checkpoint: checkpoint, Facts: facts,
	}
}

func (m *Manager) PublishCompactionLedger(ctx context.Context, intent *CompactionLedgerIntent) error {
	if intent == nil {
		return nil
	}
	if intent.Dispatch != nil {
		return intent.Dispatch(ctx, m)
	}
	if m == nil || intent.SessionID == "" || intent.Destination != m.CompactionDestination() {
		return errors.New("compaction ledger destination mismatch")
	}
	if cp := intent.Checkpoint; cp != nil {
		if cp.SessionID != intent.SessionID || cp.ID == "" || m.Ledger == nil {
			return errors.New("invalid compaction checkpoint")
		}
		if store, ok := m.Ledger.(interface {
			SaveCheckpointOnce(context.Context, artifact.Checkpoint) error
		}); ok {
			if err := store.SaveCheckpointOnce(ctx, *cp); err != nil {
				return err
			}
		} else if _, err := m.Ledger.SaveCheckpoint(ctx, *cp); err != nil {
			return err
		}
	}
	ledger := m.factLedger()
	for _, fact := range intent.Facts {
		if fact.SessionID != intent.SessionID || fact.FactID == "" {
			return errors.New("invalid compaction fact")
		}
		if _, err := ledger.Append(ctx, fact); err != nil {
			return err
		}
	}
	return nil
}
