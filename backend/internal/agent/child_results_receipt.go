package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// childResultsReceipt binds the broker's immutable generation-time identity to
// its exact rendered body. Only successful history persistence can promote it
// into consumption authority.
type childResultsReceipt struct {
	sessionID, turnID, episodeID string
	parkedAt                     time.Time
	epoch                        int
	body                         string
	persisted                    bool
}

func (loop *ReActLoop) withChildResultsReceiptSource(ctx context.Context, sessionID, toolName string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if loop == nil || loop.agent == nil || !toolregistry.IsSpellingOf(toolbroker.ToolSubagentWait, toolName) {
		return ctx
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil || coordinator.Store() == nil || !coordinator.Store().IsDurable() {
		return ctx
	}
	turnID, episodeID := strings.TrimSpace(loop.turnID), strings.TrimSpace(loop.episodeID)
	if turnID == "" {
		turnID = strings.TrimSpace(TurnIDFromContext(ctx))
	}
	if episodeID == "" {
		episodeID = strings.TrimSpace(EpisodeIDFromContext(ctx))
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || turnID == "" || episodeID == "" {
		return ctx
	}
	// Install a reader, not a snapshot. The wait flow refreshes its cohort
	// after waiting; only that generation's materializer may pin the identity.
	return toolbroker.WithAgentWaitSettlementSource(ctx, func(readCtx context.Context) *toolbroker.AgentWaitSettlement {
		record, found, err := coordinator.Store().GetTurnSuspension(readCtx, sessionID, turnID)
		if err != nil || !found || record == nil || record.SessionID != sessionID ||
			record.TurnID != turnID || record.EpisodeID != episodeID || record.ParkedAt.IsZero() {
			return nil
		}
		return &toolbroker.AgentWaitSettlement{SessionID: sessionID, TurnID: turnID, EpisodeID: episodeID,
			ParkedAt: record.ParkedAt, Epoch: record.Epoch, ObligationIDs: record.RequiredObligationIDs()}
	})
}

func bindChildResultsReceipt(result toolExecutionResult) *childResultsReceipt {
	if result.Error != "" || !toolregistry.IsSpellingOf(toolbroker.ToolSubagentWait, result.Call.Name) {
		return nil
	}
	// A JSON round-trip deliberately loses materialization evidence. Only the
	// trusted native broker path can carry this in-process attestation.
	wait, ok := result.Output.(*toolbroker.AgentWaitResult)
	if !ok || wait == nil {
		return nil
	}
	receipt := wait.MaterializedReceipt()
	if receipt == nil {
		return nil
	}
	settlement := receipt.Settlement()
	return &childResultsReceipt{sessionID: settlement.SessionID, turnID: settlement.TurnID, episodeID: settlement.EpisodeID,
		parkedAt: settlement.ParkedAt, epoch: settlement.Epoch,
		body: output.RenderFullToolResultContent(wait, "")}
}

// persistToolResultsWithReceipts makes the ordering explicit and testable. The
// in-memory persist callback and observer never attest durability: only the
// error-returning DurableTranscriptCommit can promote a verified receipt.
func (loop *ReActLoop) persistToolResultsWithReceipts(ctx context.Context, traceID, sessionID string, builder *MessageBuilder, resultHistoryStart int,
	persist func([]types.Message) error, results []toolExecutionResult, payloads []ToolResultPayload) error {
	if builder == nil {
		return nil
	}
	commit := loop.durableTranscriptCommit()
	history := builder.Messages()
	// Record the current append boundary before filtering. Old history can
	// contain identical bodies and reused call IDs, but cannot attest this read.
	currentStart := -1
	if resultHistoryStart >= 0 && resultHistoryStart <= len(history) {
		currentStart = len(DurableMessagesForPersist(history[:resultHistoryStart]))
	}
	messages := DurableMessagesForPersist(history)
	// The in-memory view/observer runs first and keeps its existing best-effort
	// semantics; it is not a durability proof.
	if persist != nil {
		if err := persist(messages); err != nil {
			return err
		}
	}
	// Check what was actually committed, not only the prompt view supplied by
	// the caller. Builder alignment and durable-reminder filtering may differ.
	// Verified candidates are not promoted yet: promotion requires the durable
	// commit port below.
	delivered := append([]toolExecutionResult(nil), results...)
	type verifiedReceipt struct {
		idx     int
		receipt *childResultsReceipt
	}
	verified := make([]verifiedReceipt, 0, len(delivered))
	for i := range delivered {
		receipt := delivered[i].childResultsReceipt
		if receipt == nil {
			continue
		}
		delivered[i].childResultsReceipt = nil
		if currentStart < 0 {
			continue
		}
		for j := len(messages) - 1; j >= currentStart; j-- {
			message := messages[j]
			if message.Role == "tool" && message.ToolCallID == delivered[i].Call.ID {
				// An older message with a reused call ID must not attest a
				// later, reduced payload.
				if receipt.body != "" && strings.Contains(message.Content, receipt.body) {
					verified = append(verified, verifiedReceipt{idx: i, receipt: receipt})
				}
				break
			}
		}
	}
	// Only an error-returning durable commit may turn verification into a
	// consumption proof. The legacy fallback keeps unit tests and non-durable
	// hosts working with their explicit persist callback; production hosts must
	// install CommitDurableTranscript, otherwise they are asserting only what
	// their legacy persist callback proves.
	if len(verified) > 0 {
		if commit != nil {
			if err := commit(ctx, messages); err != nil {
				return err
			}
		} else if persist == nil {
			for _, item := range verified {
				delivered[item.idx].childResultsReceipt = nil
			}
			verified = nil
		}
		for _, item := range verified {
			committed := *item.receipt
			committed.persisted = true
			delivered[item.idx].childResultsReceipt = &committed
		}
	}
	if err := loop.observeChildWaitResults(ctx, traceID, sessionID, delivered, payloads); err != nil && loop.agent != nil {
		loop.agent.AddError("child results consumption receipt failed: " + err.Error())
	}
	return nil
}

// markTurnResultsConsumed uses only the captured identity. In particular, an
// old wait followed by followup in the same action cannot ACK the newer epoch.
func (loop *ReActLoop) markTurnResultsConsumed(ctx context.Context, sessionID string, receipt *childResultsReceipt) (turnResultsConsumptionStatus, error) {
	if loop == nil || loop.agent == nil {
		return turnResultsConsumptionNotApplicable, nil
	}
	coordinator := loop.agent.GetSubagentBatchCoordinator()
	if coordinator == nil || coordinator.Store() == nil || !coordinator.Store().IsDurable() {
		return turnResultsConsumptionNotApplicable, nil
	}
	marker, ok := coordinator.Store().(subagentbatch.TurnResultsConsumptionCASStore)
	if !ok || marker == nil {
		return turnResultsConsumptionUnavailable, fmt.Errorf("durable batch store does not support identity-fenced turn result consumption receipts")
	}
	if receipt == nil || receipt.body == "" || !receipt.persisted {
		return turnResultsConsumptionUnavailable, nil
	}
	if receipt.sessionID != strings.TrimSpace(sessionID) {
		return turnResultsConsumptionStale, nil
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	markCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	matched, err := marker.MarkTurnResultsConsumedIfMatch(markCtx, receipt.sessionID, receipt.turnID, receipt.episodeID, receipt.parkedAt, receipt.epoch)
	if err != nil {
		return turnResultsConsumptionFailed, fmt.Errorf("mark turn results consumed (%s/%s): %w", receipt.sessionID, receipt.turnID, err)
	}
	if !matched {
		return turnResultsConsumptionStale, nil
	}
	return turnResultsConsumptionMarked, nil
}
