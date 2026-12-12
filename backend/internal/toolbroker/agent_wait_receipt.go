package toolbroker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
)

// AgentWaitSettlement is supplied only by the parent host, never by tool args.
// Together these fields identify one exact parked result segment.
type AgentWaitSettlement struct {
	SessionID     string
	TurnID        string
	EpisodeID     string
	ParkedAt      time.Time
	Epoch         int
	ObligationIDs []string
}

// AgentWaitReceipt is immutable in-process evidence for a complete native wait
// result. Unexported fields deliberately prevent a JSON round-trip (or a
// lifecycle/inspect result) from manufacturing consumption authority.
type AgentWaitReceipt struct {
	settlement  AgentWaitSettlement
	contentHash [sha256.Size]byte
}

func (r *AgentWaitReceipt) Settlement() AgentWaitSettlement {
	if r == nil {
		return AgentWaitSettlement{}
	}
	return cloneAgentWaitSettlement(r.settlement)
}

type agentWaitSettlementSourceKey struct{}
type agentWaitSettlementSnapshotKey struct{}
type agentWaitSettlementSource struct {
	read func(context.Context) *AgentWaitSettlement
}
type agentWaitSettlementSnapshot struct {
	source     *agentWaitSettlementSource
	settlement *AgentWaitSettlement
}

// WithAgentWaitSettlementSource installs a trusted, lazy identity reader. It is
// invoked while producing a result cohort, not while acknowledging that result.
func WithAgentWaitSettlementSource(ctx context.Context, read func(context.Context) *AgentWaitSettlement) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, agentWaitSettlementSourceKey{}, &agentWaitSettlementSource{read: read})
}

func readAgentWaitSettlement(ctx context.Context) *AgentWaitSettlement {
	if ctx == nil {
		return nil
	}
	source, _ := ctx.Value(agentWaitSettlementSourceKey{}).(*agentWaitSettlementSource)
	if source == nil || source.read == nil {
		return nil
	}
	settlement := source.read(ctx)
	if settlement == nil || strings.TrimSpace(settlement.SessionID) == "" ||
		strings.TrimSpace(settlement.TurnID) == "" || strings.TrimSpace(settlement.EpisodeID) == "" ||
		settlement.ParkedAt.IsZero() || settlement.Epoch < 0 || len(settlement.ObligationIDs) == 0 {
		return nil
	}
	cloned := cloneAgentWaitSettlement(*settlement)
	return &cloned
}

func cloneAgentWaitSettlement(s AgentWaitSettlement) AgentWaitSettlement {
	s.ObligationIDs = append([]string(nil), s.ObligationIDs...)
	return s
}

// Fence the ledger read as well as the subsequent result loads. Capturing only
// after a terminal ledger read could upgrade an old row to a reengaged epoch
// with the same obligation IDs. A long wait discards its initial snapshot and
// takes a fresh one before refreshing the ledger.
func snapshotAgentWaitSettlement(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	source, _ := ctx.Value(agentWaitSettlementSourceKey{}).(*agentWaitSettlementSource)
	return context.WithValue(ctx, agentWaitSettlementSnapshotKey{}, agentWaitSettlementSnapshot{
		source: source, settlement: readAgentWaitSettlement(ctx),
	})
}

func agentWaitSettlementForResult(ctx context.Context) *AgentWaitSettlement {
	if ctx == nil {
		return nil
	}
	source, _ := ctx.Value(agentWaitSettlementSourceKey{}).(*agentWaitSettlementSource)
	if snapshot, ok := ctx.Value(agentWaitSettlementSnapshotKey{}).(agentWaitSettlementSnapshot); ok && snapshot.source == source {
		// A failed capture must stay failed; never upgrade it after loading data.
		return snapshot.settlement
	}
	return readAgentWaitSettlement(ctx)
}

// MaterializedReceipt returns evidence only while the result-bearing fields
// still match the native materializer's packet. Reporting-only metadata and
// synthesis summaries are not consumption evidence.
func (r *AgentWaitResult) MaterializedReceipt() *AgentWaitReceipt {
	if r == nil || r.receipt == nil || !r.ChildrenSettled || r.PendingCount != 0 {
		return nil
	}
	digest, ok := agentWaitResultDigest(r)
	if !ok || digest != r.receipt.contentHash {
		return nil
	}
	return r.receipt
}

func sealAgentWaitReceipt(result *AgentWaitResult, settlement *AgentWaitSettlement) {
	if result == nil {
		return
	}
	result.receipt = nil
	if settlement == nil || !sameAgentWaitCohort(settlement.ObligationIDs, result.materializedCohort) {
		return
	}
	if digest, ok := agentWaitResultDigest(result); ok {
		result.receipt = &AgentWaitReceipt{settlement: cloneAgentWaitSettlement(*settlement), contentHash: digest}
	}
}

func agentWaitResultDigest(r *AgentWaitResult) ([sha256.Size]byte, bool) {
	// Include both legacy and list views: either may carry the serialized
	// result body. Obligations bind the body to its canonical cohort.
	body, err := json.Marshal(struct {
		Agent       *AgentStatusResult
		Agents      []AgentStatusResult
		Jobs        []AgentWaitJobResult
		Obligations []AgentWaitObligation
	}{r.Agent, r.Agents, r.JobResults, r.Obligations})
	return sha256.Sum256(body), err == nil
}

func sameAgentWaitCohort(expected, actual []string) bool {
	if len(expected) == 0 || len(expected) != len(actual) {
		return false
	}
	seen := make(map[string]bool, len(expected))
	for _, id := range expected {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	for _, id := range actual {
		if !seen[id] {
			return false
		}
		delete(seen, id)
	}
	return len(seen) == 0
}
