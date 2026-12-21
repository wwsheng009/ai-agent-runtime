package agentmailboxadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// ChildReportOutboxBridge adapts the execution ledger outbox to the generic
// agentmailbox.Outbox port. Relay remains responsible for retry and delivery.
type ChildReportOutboxBridge struct {
	Outbox subagentbatch.ChildReportOutboxStore
}

var _ agentmailbox.Outbox = (*ChildReportOutboxBridge)(nil)

func NewChildReportOutboxBridge(outbox subagentbatch.ChildReportOutboxStore) *ChildReportOutboxBridge {
	return &ChildReportOutboxBridge{Outbox: outbox}
}

func (b *ChildReportOutboxBridge) ListPending(ctx context.Context, now time.Time, limit int) ([]agentmailbox.PendingMessage, error) {
	if b == nil || b.Outbox == nil {
		return nil, fmt.Errorf("agentmailboxadapter: child report outbox is not configured")
	}
	snapshots, err := b.Outbox.ListPendingChildReports(ctx, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]agentmailbox.PendingMessage, 0, len(snapshots))
	for _, snapshot := range snapshots {
		msg, err := childReportMessage(snapshot)
		if err != nil {
			return nil, err
		}
		out = append(out, agentmailbox.PendingMessage{
			ExternalID: snapshot.ReportID, Message: msg, Attempts: snapshot.Attempts,
		})
	}
	return out, nil
}

func (b *ChildReportOutboxBridge) MarkPublished(ctx context.Context, reportID string, now time.Time) error {
	if b == nil || b.Outbox == nil {
		return fmt.Errorf("agentmailboxadapter: child report outbox is not configured")
	}
	if err := b.Outbox.MarkChildReportPublished(ctx, reportID, now); err != nil {
		return mapChildReportOutboxError(err, reportID)
	}
	return nil
}

func (b *ChildReportOutboxBridge) Defer(ctx context.Context, reportID string, next time.Time, reason string) error {
	if b == nil || b.Outbox == nil {
		return fmt.Errorf("agentmailboxadapter: child report outbox is not configured")
	}
	if err := b.Outbox.DeferChildReport(ctx, reportID, next, reason); err != nil {
		return mapChildReportOutboxError(err, reportID)
	}
	return nil
}

func (b *ChildReportOutboxBridge) Requeue(ctx context.Context, reportID string, now time.Time) error {
	if b == nil || b.Outbox == nil {
		return fmt.Errorf("agentmailboxadapter: child report outbox is not configured")
	}
	recovery, ok := b.Outbox.(subagentbatch.ChildReportOutboxRecoveryStore)
	if !ok || recovery == nil {
		return fmt.Errorf("agentmailboxadapter: child report outbox does not support recovery")
	}
	if err := recovery.RequeueChildReport(ctx, reportID, now); err != nil {
		return mapChildReportOutboxError(err, reportID)
	}
	return nil
}

func mapChildReportOutboxError(err error, reportID string) error {
	if errors.Is(err, subagentbatch.ErrChildReportNotFound) {
		return fmt.Errorf("%w: %s", agentmailbox.ErrOutboxMessageNotFound, reportID)
	}
	return err
}

func childReportMessage(snapshot subagentbatch.ChildReportSnapshot) (agentmailbox.Message, error) {
	var result *subagentbatch.TaskResult
	if len(snapshot.ResultJSON) > 0 {
		var decoded subagentbatch.TaskResult
		if err := json.Unmarshal(snapshot.ResultJSON, &decoded); err != nil {
			return agentmailbox.Message{}, fmt.Errorf("agentmailboxadapter: decode child report result %s: %w", snapshot.ReportID, err)
		}
		result = &decoded
	}
	finishedAt := snapshot.FinishedAt
	batch := subagentbatch.SubagentBatch{
		BatchID:         snapshot.BatchID,
		ParentSessionID: snapshot.ParentSessionID,
		ParentTurnID:    snapshot.ParentTurnID,
		UpdatedAt:       finishedAt,
	}
	task := subagentbatch.SubagentTaskRecord{
		TaskID:         snapshot.TaskID,
		ChildSessionID: snapshot.ChildSessionID,
		Role:           snapshot.Role,
		TaskSubject:    snapshot.TaskSubject,
		Status:         snapshot.Status,
		Attempt:        snapshot.Attempt,
		Version:        snapshot.TaskVersion,
		ArtifactRef:    snapshot.ArtifactRef,
		ErrorClass:     snapshot.ErrorClass,
		ErrorCode:      snapshot.ErrorCode,
		ResultSummary:  append([]byte(nil), snapshot.ResultJSON...),
		UpdatedAt:      finishedAt,
	}
	if !finishedAt.IsZero() {
		finished := finishedAt
		task.FinishedAt = &finished
	}
	msg, ok, err := TaskReport(batch, task, result)
	if err != nil {
		return agentmailbox.Message{}, err
	}
	if !ok {
		return agentmailbox.Message{}, fmt.Errorf("agentmailboxadapter: snapshot %s is not terminal", snapshot.ReportID)
	}
	return msg, nil
}
